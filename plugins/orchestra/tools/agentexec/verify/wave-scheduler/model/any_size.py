# The formulas of any-size.smt2 in plain Python: every state of two packages that satisfies the invariant, reachable or not, is taken through
# every step; three packages are sampled. any-size.smt2 beside it is the solver's check; this is the second opinion on the same formulas. python3 any_size.py
import itertools, random
PEND,CHO,RUN,FIN,INT,FAIL=range(6)
INFL={CHO,RUN,FIN}; TREE={RUN,FIN,INT}
def inv(N,dep,ov,st,sees,stop,at):
    for p in range(N):
        if stop and st[p]!=PEND and not at[p]: return "stop"
        for q in range(N):
            if dep[p][q]:
                if st[p] in TREE and not sees[p][q]: return "dependency"
                if st[p]==CHO and st[q]!=INT: return "dependency-chosen"
            if p!=q and ov[p][q] and st[p] in INFL and st[q] in INFL: return "overlap"
            if sees[p][q] and st[q]!=INT: return "sees"
    return ""
def steps(N,dep,ov,st,sees,stop,at,wrong=""):
    R=range(N)
    if not stop or wrong=="ignoreStop":
        for sel in itertools.product((0,1),repeat=N):
            S=[p for p in R if sel[p]]
            if not S: continue
            if any(st[p]!=PEND for p in S): continue
            if wrong!="ignoreDependency" and any(dep[p][q] and st[q]!=INT for p in S for q in R): continue
            if wrong!="ignoreOverlap" and any(p!=q and ov[p][q] and (st[q] in INFL or sel[q]) for p in S for q in R): continue
            yield "choose",[CHO if sel[p] else st[p] for p in R],sees,stop,at
    for x in R:
        if st[x]==CHO:
            s2=[list(r) for r in sees]; s2[x]=[st[q]==INT for q in R]
            yield "start",[RUN if p==x else st[p] for p in R],s2,stop,at
        if st[x]==RUN:
            yield "finish",[FIN if p==x else st[p] for p in R],sees,stop,at
            yield "fail",[FAIL if p==x else st[p] for p in R],sees,stop,at
        if st[x] in (FAIL,RUN): yield "handBack",[PEND if p==x else st[p] for p in R],sees,stop,at
        if st[x]==FIN: yield "integrate",[INT if p==x else st[p] for p in R],sees,stop,at
    if not stop: yield "stop",st,sees,True,[st[p]!=PEND for p in R]
    # a new run: chosen goes back; a running package's tree has changes (finished) or not (pending)
    for keep in itertools.product((0,1),repeat=N):
        yield "resume",[PEND if st[p]==CHO or (st[p]==RUN and not keep[p]) else FIN if st[p]==RUN else st[p] for p in R],sees,False,at
def sym(N,bits):
    m=[[False]*N for _ in range(N)]
    for (i,j),b in zip(itertools.combinations(range(N),2),bits): m[i][j]=m[j][i]=bool(b)
    return m
def run(N,states,wrong=""):
    n=0; bad={}; seen=set()
    for dep,ov,st,sees,stop,at in states:
        if inv(N,dep,ov,st,sees,stop,at): continue
        n+=1
        for a,s2,e2,p2,t2 in steps(N,dep,ov,st,sees,stop,at,wrong):
            seen.add(a)
            r=inv(N,dep,ov,s2,e2,p2,t2)
            if r: bad.setdefault((a,r),(dep,ov,st,sees,stop,at,s2))
    return n,seen,bad
def allstates(N):
    B=(False,True)
    for d in itertools.product(B,repeat=N*N):
        dep=[list(d[i*N:i*N+N]) for i in range(N)]
        for o in itertools.product(B,repeat=N*(N-1)//2):
            ov=sym(N,o)
            for st in itertools.product(range(6),repeat=N):
                for s in itertools.product(B,repeat=N*N):
                    sees=[list(s[i*N:i*N+N]) for i in range(N)]
                    yield dep,ov,list(st),sees,False,[False]*N
                    for at in itertools.product(B,repeat=N): yield dep,ov,list(st),sees,True,list(at)
def sample(N,k):
    rnd=random.Random(3)
    for _ in range(k):
        dep=[[rnd.random()<.3 for _ in range(N)] for _ in range(N)]
        ov=sym(N,[rnd.random()<.4 for _ in range(N*(N-1)//2)])
        st=[rnd.randrange(6) for _ in range(N)]
        sees=[[st[q]==INT and rnd.random()<.8 for q in range(N)] for _ in range(N)]
        stop=rnd.random()<.5; at=[rnd.random()<.7 or st[p]!=PEND for p in range(N)]
        yield dep,ov,st,sees,stop,at
for w in ("","ignoreDependency","ignoreOverlap","ignoreStop"):
    n,seen,bad=run(2,allstates(2),w); print("N=2 exhaustive",w or "reference","states",n,"steps",sorted(seen),"broken by",sorted(bad))
    n,seen,bad=run(3,sample(3,200000),w); print("N=3 sampled   ",w or "reference","states",n,"broken by",sorted(bad))
